package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

func TestTheNarrowedVerbatimRuleIsSound(t *testing.T) {
	t.Parallel()
	documents, edits, spliced, refused := 0, 0, 0, 0
	check := func(name string, tree *Node) {
		t.Helper()
		markdown, offsets, layout, err := RenderWithLayout(tree)
		if err != nil {
			t.Fatalf("%s: render: %v", name, err)
		}
		documents++
		groups, _, wholeErr := renderingGroups(markdown, layout)
		if wholeErr != nil {
			refused++
		}
		local := layout.incremental && layout.flaggedCause() == ""
		if local && wholeErr == nil {
			for index, block := range asWritten(tree).Children {
				own := markdown[layout.start(index):layout.ends[index]]
				nodes, _, _, err := readBlockAtItsPlace(own, index == 0, blockStandIns(own, layout.footnoteKeys()))
				if err != nil {
					t.Fatalf("%s block %d: local read refused %v; whole accepts", name, index, err)
				}
				if difference := readDifference(blocksAlone(groups[index]), blocksAlone(nodes), skip{}); difference != "" {
					t.Fatalf("%s block %d: local parse differs from whole: %s\n%s", name, index, difference, markdown)
				}
				if VerbatimTextCause(block, index == 0) != "" {
					if difference := readDifference(blocksAlone([]*Node{block}), blocksAlone(nodes), skip{}); difference != "" {
						t.Fatalf("%s block %d: unflagged writer reads differently: %s", name, index, difference)
					}
				}
			}
		}
		for index, block := range tree.Children {
			changed := edited(block)
			if changed == nil {
				continue
			}
			next := replaceBlocks(tree, map[int]*Node{index: changed})
			runs := changedRuns(len(tree.Children), []int{index})
			edits++
			read := func(index int) (*Node, error) { return next.Children[index], nil }
			if got, positions, held, ok := layout.Splice(markdown, offsets, runs, read, nil); ok {
				assertSpliceAnswer(t, next, got, positions, held)
			}
			got, positions, held, ok, cause, _ := layout.AgentSplice(markdown, offsets, runs, read, nil)
			if ok {
				spliced++
				assertSpliceAnswer(t, next, got, positions, held)
			} else if flagged := layout.flaggedCause(); flagged != "" && cause != flagged {
				t.Errorf("%s: flagged writer declines with %q, want %q", name, cause, flagged)
			}
			if layout.flaggedCause() != "" && ok || layout.folded && ok {
				t.Errorf("%s: unsafe contextual reading spliced", name)
			}
		}
	}
	corpus := corpusMarkdown(t)
	for _, shape := range corpus {
		tree, err := Parse(shape.markdown)
		if err != nil {
			t.Fatalf("%s: %v", shape.name, err)
		}
		check(shape.name, tree)
	}
	const seed, cases = uint64(743003), 256
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	probes := narrowedProbes()
	for generated := range cases {
		probe := cloneNode(probes[rng.IntN(len(probes))].block)
		switch rng.IntN(5) {
		case 0:
			probe = &Node{Type: "blockquote", Children: []*Node{probe}}
		case 1:
			probe = bulletList(false, listItem(false, paragraph("item"), probe))
		case 2:
			probe = footnoteDefinition("n", probe)
		case 3:
			probe = &Node{Type: "callout", Attrs: Attrs{BlockID: Some(fmt.Sprintf("generated-%d", generated)), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{probe}}
		}
		blocks := []*Node{paragraph("intro"), probe, paragraph("follower")}
		if rng.IntN(2) == 0 {
			blocks = append(blocks, footnoteDefinition("n", paragraph("note")))
		}
		check(fmt.Sprintf("generated %d", generated), blocksAlone(blocks))
	}
	t.Logf("corpus shapes %d; seed %d; generated cases %d; documents %d; edits %d; agent splices %d; whole parse refusals %d", len(corpus), seed, cases, documents, edits, spliced, refused)
}
