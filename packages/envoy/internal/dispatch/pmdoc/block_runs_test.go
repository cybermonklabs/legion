package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

type blockEditor struct {
	t      *testing.T
	random *rand.Rand
	minted int
}

func (e *blockEditor) mint() string {
	e.minted++
	return fmt.Sprintf("minted-%d", e.minted)
}

func (e *blockEditor) edit(before *Node, edits int) (after *Node, names []string) {
	after = cloneNode(before)
	seen := map[string]bool{}
	for _, block := range after.Children {
		if seen[block.ID()] || block.ID() == "" {
			block.Attrs.BlockID = Some(e.mint())
			names = append(names, "stamp")
		}
		seen[block.ID()] = true
	}
	texts := insertionsFor(before)
	for range edits {
		at := e.random.IntN(len(after.Children))
		block := after.Children[at]
		kind := []string{"change", "ids", "insert", "delete", "move", "type"}[e.random.IntN(6)]
		switch kind {
		case "change":
			mutate(block, mutationKinds[e.random.IntN(len(mutationKinds))], e.random, texts)
		case "ids":
			for _, child := range block.Children {
				Walk(child, func(node *Node) bool {
					if node.ID() != "" {
						node.Attrs.BlockID = Some(e.mint())
					}
					return true
				})
			}
		case "insert":
			after.Children = slices.Insert(after.Children, at, e.another(before))
		case "delete":
			if len(after.Children) > 1 {
				after.Children = slices.Delete(after.Children, at, at+1)
			}
		case "move":
			after.Children = slices.Delete(after.Children, at, at+1)
			after.Children = slices.Insert(after.Children, e.random.IntN(len(after.Children)+1), block)
		case "type":
			other := e.another(before)
			other.Attrs.BlockID = block.Attrs.BlockID
			after.Children[at] = other
		}
		names = append(names, kind)
	}
	return after, names
}

func (e *blockEditor) another(doc *Node) *Node {
	blocks := insertedBlocks(e.t, doc, e.mint)
	return blocks[e.random.IntN(len(blocks))]
}

func (e *blockEditor) breakIDs(doc *Node) {
	block := doc.Children[e.random.IntN(len(doc.Children))]
	id := block.Attrs.BlockID
	if e.random.IntN(2) == 0 {
		block.Attrs.BlockID = Attr[string]{}
	} else {
		block.Attrs.BlockID = doc.Children[0].Attrs.BlockID
	}
	if _, _, _, err := RenderWithLayout(doc); (err == nil) != eachTypedBlockHasItsOwnID(doc) {
		panic(fmt.Sprintf("PROBE own ids: %v", err))
	}
	if !eachTypedBlockHasItsOwnID(doc) {
		block.Attrs.BlockID = id
	}
}

func eachTypedBlockHasItsOwnID(doc *Node) bool {
	named := map[string]bool{"": true}
	own := true
	Walk(doc, func(node *Node) bool {
		if IsTypedBlock(node.Type) {
			own = own && !named[node.ID()]
			named[node.ID()] = true
		}
		return own
	})
	return own
}

func TestRunsSpliceToTheWholeRender(t *testing.T) {
	t.Parallel()
	type source struct {
		name   string
		doc    *Node
		trials int
		corpus bool
	}
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7364, 1))}
	var sources []source
	for _, size := range []int{1, 20_000, 60_000} {
		sources = append(sources, source{fmt.Sprintf("a generated document of %d bytes", size), generatedDocument(t, size), 60, false})
	}
	for _, corpus := range corpusMarkdown(t) {
		if doc, err := Parse(corpus.markdown); err == nil && len(doc.Children) > 0 {
			sources = append(sources, source{corpus.name, doc, 4, true})
		}
	}
	tally := newSpliceTally()
	attempts := 0
	for index, source := range sources {
		tally.countDocument()
		attempts += source.trials
		if source.corpus {
			tally.countDocument()
			attempts += source.trials
		}
		for trial := range source.trials {
			before := cloneNode(source.doc)
			for _, block := range before.Children {
				block.Attrs.BlockID = Some(editor.mint())
			}
			if trial%4 == 3 {
				editor.breakIDs(before)
			}
			markdown, offsets, layout, err := RenderWithLayout(before)
			if err != nil {
				t.Fatalf("%s: %v", source.name, err)
			}
			rendered := &RenderedDocument{Tree: before, Markdown: markdown, Offsets: offsets, Layout: layout, Schema: ServedSchema()}
			after, edits := editor.edit(before, 1+editor.random.IntN(5))
			name := fmt.Sprintf("%s, trial %d, %v", source.name, trial, edits)
			runs := rendered.RunsTo(after)
			if written := assertRunsAre(t, name, runs, before, after); written > len(edits) {
				t.Errorf("%s: the runs %v write %d blocks for %d edits", name, runs, written, len(edits))
			}
			tally.count(edits[len(edits)-1], false, assertSpliceIsWhole(t, name, markdown, offsets, layout, before, after, runs))
			if source.corpus {
				prefix := fmt.Sprintf("runs-context-%d-%d-", index, trial)
				wrap := func(doc *Node) *Node {
					wrapped := cloneNode(doc)
					children := []*Node{{
						Type:     "paragraph",
						Attrs:    Attrs{BlockID: Some(prefix + "before")},
						Children: []*Node{{Type: "text", Text: "Unchanged context before the corpus document."}},
					}}
					children = append(children, wrapped.Children...)
					wrapped.Children = append(children, &Node{
						Type:     "paragraph",
						Attrs:    Attrs{BlockID: Some(prefix + "after")},
						Children: []*Node{{Type: "text", Text: "Unchanged context after the corpus document."}},
					})
					return wrapped
				}
				contextBefore, contextAfter := wrap(before), wrap(after)
				contextMarkdown, contextOffsets, contextLayout, err := RenderWithLayout(contextBefore)
				if err != nil {
					t.Fatalf("%s with context: %v", name, err)
				}
				contextRendered := &RenderedDocument{
					Tree: contextBefore, Markdown: contextMarkdown, Offsets: contextOffsets,
					Layout: contextLayout, Schema: ServedSchema(),
				}
				contextName := name + " with context"
				contextRuns := contextRendered.RunsTo(contextAfter)
				if written := assertRunsAre(t, contextName, contextRuns, contextBefore, contextAfter); written > len(edits) {
					t.Errorf("%s: the runs %v write %d blocks for %d edits", contextName, contextRuns, written, len(edits))
				}
				tally.count(edits[len(edits)-1], false, assertSpliceIsWhole(t, contextName, contextMarkdown, contextOffsets, contextLayout, contextBefore, contextAfter, contextRuns))
			}
		}
	}
	tally.log(t, "runs")
	if tally.trials != attempts {
		t.Errorf("ran %d attempts, want %d", tally.trials, attempts)
	}
	if 2*tally.spliced < tally.trials {
		t.Errorf("%d of %d edits were spliced, want at least half", tally.spliced, tally.trials)
	}
}

func assertRunsAre(t *testing.T, name string, runs []BlockRun, before, after *Node) (written int) {
	t.Helper()
	if blocks, ok := newBlocks(runs, len(before.Children)); !ok || blocks != len(after.Children) {
		t.Fatalf("%s: the runs %v do not lead from %d blocks to %d", name, runs, len(before.Children), len(after.Children))
	}
	old, next := before.Children, after.Children
	for _, run := range runs {
		for range run.Blocks {
			switch run.Edit {
			case BlockKept:
				if !old[0].EqualWithBlockIDs(next[0]) {
					t.Errorf("%s: the runs %v keep %q, which the edit changed", name, runs, old[0].ID())
				}
				old, next = old[1:], next[1:]
			case BlockChanged:
				if old[0].ID() != next[0].ID() || old[0].EqualWithBlockIDs(next[0]) {
					t.Errorf("%s: the runs %v change %q into %q, want one block that the edit changed", name, runs, old[0].ID(), next[0].ID())
				}
				old, next, written = old[1:], next[1:], written+1
			case BlockDeleted:
				old = old[1:]
			case BlockInserted:
				next, written = next[1:], written+1
			}
		}
	}
	return written
}
