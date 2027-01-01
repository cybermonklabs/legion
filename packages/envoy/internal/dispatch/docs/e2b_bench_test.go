package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func largePlan(b *testing.B) *pmdoc.Node {
	b.Helper()
	sentence := strings.TrimSpace(strings.Repeat("The quick brown fox **jumps** over the lazy dog. ", 6))
	var markdown strings.Builder
	for section := 0; markdown.Len() < 1<<20; section++ {
		fmt.Fprintf(&markdown, "## Section %[1]d\n\nParagraph %[1]d. %[2]s\n\n- item %[1]d one: %[2]s\n- item %[1]d two\n\n", section, sentence)
		fmt.Fprintf(&markdown, ":::plan_task{#t%[1]d}\nTask %[1]d. %[2]s\n:::\n\n", section, sentence)
		if section%10 == 0 {
			fmt.Fprintf(&markdown, ":::ask{#a%[1]d urgency=\"med\" multiple=\"false\"}\nQuestion %[1]d?\n\n- one: First.\n- two: Second.\n:::\n\n", section)
			fmt.Fprintf(&markdown, "| table %[1]d | b | c |\n| --- | --- | --- |\n| row %[1]d | b | c |\n| last %[1]d | b | c |\n\n", section)
		}
	}
	tree, err := pmdoc.Parse(markdown.String())
	if err != nil {
		b.Fatal(err)
	}
	return pmdoc.WithBlockIDs(tree)
}

func changedBlocks(tree *pmdoc.Node, nodeType string, places ...int) *pmdoc.Node {
	blocks := slices.Clone(tree.Children)
	for _, place := range places {
		for blocks[place].Type != nodeType {
			place++
		}
		block := blocks[place].Clone()
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if node.Type == "text" {
				node.Text = "changed " + node.Text
				return false
			}
			return true
		})
		blocks[place] = block
	}
	return &pmdoc.Node{Type: "doc", Children: blocks}
}

func BenchmarkE2b(b *testing.B) {
	tree := largePlan(b)
	half, all := len(tree.Children)/2, len(tree.Children)
	nodes := 0
	pmdoc.Walk(tree, func(*pmdoc.Node) bool { nodes++; return true })
	b.Logf("%d blocks, %d nodes", all, nodes)
	inserted := slices.Insert(slices.Insert(slices.Clone(tree.Children), all-3, tree.Children[1].Clone()), 3, tree.Children[1].Clone())
	moved := slices.Clone(tree.Children)
	moved[1], moved[all-2] = moved[all-2], moved[1]
	edits := []struct {
		name  string
		after *pmdoc.Node
	}{
		{"prose", changedBlocks(tree, "paragraph", half)},
		{"question", changedBlocks(tree, "ask", half)},
		{"two apart", changedBlocks(tree, "paragraph", 1, all-20)},
		{"two inserted apart", pmdoc.WithBlockIDs(&pmdoc.Node{Type: "doc", Children: inserted})},
		{"two swapped", &pmdoc.Node{Type: "doc", Children: moved}},
		{"another tree", tree.Clone()},
	}
	valid, err := pmdoc.ValidateDocument(tree, "bench")
	if err != nil {
		b.Fatal(err)
	}
	for _, edit := range edits {
		b.Run("DifferingBlocks/"+edit.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				pmdoc.DifferingBlocks(tree, edit.after)
			}
		})
		b.Run("ValidateDocument/"+edit.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				_, _ = pmdoc.ValidateDocument(edit.after, "bench")
			}
		})
		b.Run("ValidateEdit/"+edit.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				_, _ = valid.ValidateEdit(edit.after, "bench")
			}
		})
	}
	for _, edit := range edits[:2] {
		for _, check := range checksOfAnEdit {
			b.Run(check.name+"/"+edit.name+"/whole", func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					check.answer(tree, edit.after)
				}
			})
			b.Run(check.name+"/"+edit.name+"/changed", func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					check.answer(pmdoc.DifferingBlocks(tree, edit.after))
				}
			})
		}
	}
	b.Run("stampAskBlockIDs", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			stampAskBlockIDs(tree)
		}
	})
	b.Run("keptAskBlocks/whole", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			wholeDocumentHoldsAKeptAsk(tree)
		}
	})
	b.Run("keptAskBlocks/typed", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			_, _ = keptAskBlocks(context.Background(), askedTx{}, "document", tree)
		}
	})
	b.Run("refuseUnreadableReplacement", func(b *testing.B) {
		b.ReportAllocs()
		at := slices.IndexFunc(tree.Children[half:], func(block *pmdoc.Node) bool { return block.Type == "paragraph" }) + half
		for range b.N {
			if err := refuseUnreadableReplacement(valid, edits[0].after, matchBlocks{first: at, last: at, blocks: all}, "changed", blockReadBacks{}); err != nil {
				b.Fatal(err)
			}
		}
	})

	stored := crdt.New(crdt.WithClientID(1))
	if err := stored.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, stored.GetXmlFragment(fragmentName), tree) }); err != nil {
		b.Log(err)
	}
}

func BenchmarkE2bFork(b *testing.B) {
	tree := largePlan(b)
	half := len(tree.Children) / 2
	for tree.Children[half].Type != "paragraph" {
		half++
	}
	mark := pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("m1"), By: pmdoc.Some("user:alice")}}}
	tree.Children[half].Children[0].Marks = append(tree.Children[half].Children[0].Marks, mark)
	stored := crdt.New(crdt.WithClientID(1))
	fragment := stored.GetXmlFragment(fragmentName)
	if err := stored.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		b.Fatal(err)
	}
	update := crdt.EncodeStateAsUpdateV1(stored, nil)
	fork := func() *crdt.Doc {
		doc := crdt.New(crdt.WithClientID(2))
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			b.Fatal(err)
		}
		return doc
	}
	within := map[pmdoc.MarkRef][]pmdoc.Range{{Type: "proofComment", ID: "m1"}: nil}
	b.Run("placeOnFork/whole", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			b.StopTimer()
			doc := fork()
			b.StartTimer()
			if _, err := wholePlacesOnFork(doc, within); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("placeOnFork/changed", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			b.StopTimer()
			doc := fork()
			before, err := treeOfUnshared(doc)
			if err != nil {
				b.Fatal(err)
			}
			op := &liveOperation{write: &liveWrite{}, fork: doc}
			b.StartTimer()
			if _, err := (&Service{}).keepMarksOnFork(op, before, within); err != nil {
				b.Fatal(err)
			}
		}
	})
	doc := fork()
	since := doc.StateVector()[doc.ClientID()]
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, doc.GetXmlFragment(fragmentName), changedBlocks(tree, "paragraph", half))
	}); err != nil {
		b.Fatal(err)
	}
	b.Run("authored/whole", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if found, err := pmdoc.AuthoredTextRuns(doc.GetXmlFragment(fragmentName), doc.ClientID(), since, nil); err != nil || len(found) != 1 {
				b.Fatal(found, err)
			}
		}
	})
	b.Run("authored/since", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			if found, err := pmdoc.AuthoredTextSince(doc.GetXmlFragment(fragmentName), doc.ClientID(), since); err != nil || len(found) != 1 {
				b.Fatal(found, err)
			}
		}
	})
}
