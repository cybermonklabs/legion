package pmdoc

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// alignCostReads is the bound c of the alignment's equality reads, at most c·(N+d) for N nodes in
// both trees and d edited blocks: each node is confirmed by one shallow read against the first
// node of its hash, and nothing else reads a node, so 2 leaves room for a hash shared by two
// contents and fails on a read per pair of blocks.
const alignCostReads = 2

// alignCostWall bounds the alignment of the timed shapes, which the count of reads does not
// cover: a map or subsequence walk that grows with the square of the blocks takes many seconds
// to minutes there, and a linear one well under a second even on a shared machine.
const alignCostWall = 2 * time.Second

// The upload's alignment reads each node a bounded number of times, whatever the document holds:
// a long table uploaded unchanged, many equal paragraphs between two unique ends it swaps, many
// blocks of one text that only an attribute tells apart - code blocks of distinct languages and
// callouts of distinct names - with one paragraph inserted, and many paragraphs reversed, unique
// or each text written twice, where the distance a walk covers is the whole document, so the
// walk reaches the budget (alignBudget) and the alignment pairs without it. The test is not
// parallel, so the timed shapes run alone.
func TestTheUploadAlignmentReadsEachNodeABoundedNumberOfTimes(t *testing.T) {
	var table strings.Builder
	table.WriteString("| Name | Value |\n| --- | --- |\n")
	for row := range 2_000 {
		fmt.Fprintf(&table, "| row %d | value %d |\n", row, row)
	}
	repeated := func(count int, block func(int) string, inserted string) string {
		var markdown strings.Builder
		for index := range count {
			if index == count/2 && inserted != "" {
				markdown.WriteString(inserted + "\n\n")
			}
			markdown.WriteString(block(index) + "\n\n")
		}
		return markdown.String()
	}
	paragraphs := func(first, last string) string {
		return first + "\n\n" + repeated(6_000, func(int) string { return "Same paragraph." }, "") + last + "\n"
	}
	code := func(index int) string { return fmt.Sprintf("```lang%d\nsame()\n```", index) }
	callout := func(index int) string { return fmt.Sprintf(":::callout{#c%d}\nOne body.\n:::", index) }
	text := func(texts int) func(int) string {
		return func(index int) string { return fmt.Sprintf("P paragraph %d with words of its own.", index%texts) }
	}
	reversed := func(block func(int) string) func(int) string {
		return func(index int) string { return block(6_000 - 1 - index) }
	}
	for _, shape := range []struct {
		name         string
		live, upload string
		edited       int
		timed        bool
		// someUnpaired says the shape leaves live blocks without a pair: a reversal of texts
		// written twice falls back to the common ends of one sub-gap, which hold none.
		someUnpaired bool
	}{
		{name: "a table of 2,000 rows uploaded unchanged", live: table.String(), upload: table.String()},
		{name: "6,000 equal paragraphs whose two unique ends swap", live: paragraphs("Start unique.", "End unique."), upload: paragraphs("End unique.", "Start unique."), edited: 2},
		{name: "6,000 code blocks of one text in distinct languages, with one paragraph inserted",
			live: repeated(6_000, code, ""), upload: repeated(6_000, code, "Inserted paragraph."), edited: 1, timed: true},
		{name: "4,000 named callouts of one body, with one paragraph inserted",
			live: repeated(4_000, callout, ""), upload: repeated(4_000, callout, "Inserted paragraph."), edited: 1},
		{name: "6,000 unique paragraphs reversed",
			live: repeated(6_000, text(6_000), ""), upload: repeated(6_000, reversed(text(6_000)), ""), timed: true},
		{name: "6,000 paragraphs of 3,000 texts, each written twice, reversed",
			live: repeated(6_000, text(3_000), ""), upload: repeated(6_000, reversed(text(3_000)), ""), timed: true, someUnpaired: true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			parsed, err := Parse(shape.live)
			if err != nil {
				t.Fatal(err)
			}
			live := StripAnchorMarks(parsed)
			next, err := parseUnstamped(shape.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			written := writtenBlockIDs(next)
			started := time.Now()
			alignment := alignUpload(live, next, written)
			took := time.Since(started)
			nodes := 0
			for _, tree := range []*Node{live, next} {
				alignRefWalk(tree, func(*Node) { nodes++ })
			}
			bound := alignCostReads * (nodes + shape.edited)
			t.Logf("%d nodes, %d edited blocks: %d equality reads (at most %d), walks charged %d of %d, fell back %t, %v",
				nodes, shape.edited, alignment.reads, bound, alignment.charged, alignBudget, alignment.fellBack, took)
			if alignment.reads > bound {
				t.Errorf("the alignment made %d equality reads over %d nodes and %d edited blocks, want at most %d", alignment.reads, nodes, shape.edited, bound)
			}
			// Every live block keeps a pair, so the bound is not met by pairing less.
			if blocks := len(blockPaths(live)); !shape.someUnpaired && len(alignment.pairs) != blocks {
				t.Errorf("the alignment pairs %d of the %d live blocks, want each", len(alignment.pairs), blocks)
			}
			if shape.timed && took > alignCostWall {
				t.Errorf("the alignment took %v, want at most %v", took, alignCostWall)
			}
		})
	}
}
