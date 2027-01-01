package docs

import (
	"context"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func largePlan(b *testing.B) *pmdoc.Node {
	b.Helper()
	tree, err := pmdoc.Parse(largePlanMarkdown())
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
	after := edits[0].after
	changed, err := valid.ValidateEdit(after, "bench")
	if err != nil {
		b.Fatal(err)
	}
	for _, left := range []struct {
		name string
		run  func()
	}{
		{"BlockIDRepairCount", func() { pmdoc.BlockIDRepairCount(tree) }},
		{"WithBlockIDs", func() { pmdoc.WithBlockIDs(after) }},
		{"SettleDerived", func() { pmdoc.SettleDerived(tree, after, nil) }},
		{"SameToken", func() { _, _ = pmdoc.SameToken(tree, after) }},
		{"validToken", func() { _, _ = validToken(changed) }},
		{"marksOnSeveralTexts", func() { marksOnSeveralTexts(tree) }},
		{"anchoredMarkSplits", func() { anchoredMarkSplits(tree) }},
		{"anchorText", func() { anchorText(after) }},
	} {
		b.Run("left/"+left.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				left.run()
			}
		})
	}
	b.Run("refuseUnreadableReplacement", func(b *testing.B) {
		b.ReportAllocs()
		at := slices.IndexFunc(tree.Children[half:], func(block *pmdoc.Node) bool { return block.Type == "paragraph" }) + half
		for range b.N {
			if err := refuseUnreadableReplacement(valid, edits[0].after, matchBlocks{first: at, last: at, blocks: all}, "changed", blockReadBacks{}); err != nil {
				b.Fatal(err)
			}
		}
	})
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
	since, written := doc.StateVector()[doc.ClientID()], doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, written, changedBlocks(tree, "paragraph", half))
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
