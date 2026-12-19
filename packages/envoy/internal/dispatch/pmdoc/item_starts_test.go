package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// lineStartsOf is the offset in markdown of the start of each line that begins with one of
// prefixes.
func lineStartsOf(markdown string, prefixes ...string) []int {
	var starts []int
	at := 0
	for _, line := range strings.SplitAfter(markdown, "\n") {
		for _, prefix := range prefixes {
			if strings.HasPrefix(line, prefix) {
				starts = append(starts, at)
				break
			}
		}
		at += len(line)
	}
	return starts
}

// A list whose first item is empty stays one list over the ordered list its content starts, as
// Dispatch's own parser reads it (emptyItemGuard), so its items are the empty one and each item
// under it: 151 for 150 children, each at the start of its line.
func TestItemStartsReadsAnEmptyFirstItemAsOneListOverItsChildren(t *testing.T) {
	t.Parallel()
	var lines []string
	for i := range 150 {
		lines = append(lines, fmt.Sprintf("  1. child %d", i))
	}
	markdown := "# Report\n\n-\n" + strings.Join(lines, "\n") + "\n"
	blocks, err := ItemStarts(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 || blocks[0].Type != "heading" || blocks[0].Start != 0 || blocks[1].Type != "bullet_list" || blocks[1].Start != len("# Report\n\n") {
		t.Fatalf("blocks %+v, want the heading and one bullet list after it", blocks)
	}
	if want := lineStartsOf(markdown, "-", "  1. "); !slices.Equal(blocks[1].Items, want) {
		t.Errorf("the list's items start at %v, want the 151 lines of its items %v", blocks[1].Items, want)
	}
}

// Each top-level block starts where ParseWithSourceStarts says it does, across blocks Dispatch
// reads over empty lines (a fence, a typed block, a footnote definition, a loose list), and a
// table's rows and a list's items at every depth start at their lines, a table's header row
// apart.
func TestItemStartsStartsEachBlockWhereParseWithSourceStartsDoes(t *testing.T) {
	t.Parallel()
	markdown := "# Heading\nLead.\n\n```text\na\n\nb\n```\n\n:::callout{kind=\"note\" title=\"note\"}\none\n\ntwo\n:::\n\n" +
		"[^1]: first\n\n    second\n\n- a\n  - b\n\n- c\n\n| x | y |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n\nSee [^1].\n"
	blocks, err := ItemStarts(markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc, starts, err := ParseWithSourceStarts(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != len(doc.Children) {
		t.Fatalf("%d blocks, want ParseWithSourceStarts' %d", len(blocks), len(doc.Children))
	}
	for i, block := range blocks {
		if block.Type != doc.Children[i].Type || block.Start != starts[i] {
			t.Errorf("block %d is a %s at %d, want ParseWithSourceStarts' %s at %d", i, block.Type, block.Start, doc.Children[i].Type, starts[i])
		}
	}
	items := map[string][]int{}
	for _, block := range blocks {
		if len(block.Items) > 0 {
			items[block.Type] = block.Items
		}
	}
	want := map[string][]int{"bullet_list": lineStartsOf(markdown, "- ", "  - "), "table": lineStartsOf(markdown, "| 1 ", "| 3 ")}
	if fmt.Sprint(items) != fmt.Sprint(want) {
		t.Errorf("rows and items %v, want %v", items, want)
	}
}

// ItemStarts holds markdown to no element bound: a table that weighs past it, which
// ParseWithSourceStarts refuses, is read with every row.
func TestItemStartsReadsATablePastTheElementBound(t *testing.T) {
	t.Parallel()
	markdown := "| x | y |\n| --- | --- |\n" + strings.Repeat("| 1 | `a` |\n", 20000)
	if _, _, err := ParseWithSourceStarts(markdown); err == nil {
		t.Fatal("ParseWithSourceStarts reads the table, want it refused past the element bound")
	}
	blocks, err := ItemStarts(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0].Type != "table" || !slices.Equal(blocks[0].Items, lineStartsOf(markdown, "| 1 ")) {
		t.Fatalf("blocks of %d (first %+v), want one table of 20000 rows", len(blocks), blocks[:min(1, len(blocks))])
	}
}
