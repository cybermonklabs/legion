package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func BenchmarkUpdateReplacingEveryOtherBlock(b *testing.B) {
	for _, shape := range []string{"alternating", "1MiB"} {
		b.Run(shape, func(b *testing.B) {
			for _, runs := range []int{64, 128, 256, 512} {
				b.Run(fmt.Sprintf("runs=%d", runs), func(b *testing.B) {
					var old, next *Node
					bytesReplaced := runs * len("a\n\n")
					if shape == "alternating" {
						old, next = alternatingBlocks(2*runs), paragraphsOf(slices.Repeat([]string{"a"}, 2*runs)...)
					} else {
						old, next, bytesReplaced = scatteredProse(runs)
					}
					want := scatteredReplacement(b, next)
					for b.Loop() {
						b.StopTimer()
						doc, fragment, err := scatteredSeed(cloneNode(old))
						if err != nil {
							b.Fatal(err)
						}
						b.StartTimer()
						err = replaceScattered(doc, fragment, want)
						if err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*runs), "ns/run")
					b.ReportMetric(float64(runs), "blocks/op")
					b.ReportMetric(float64(bytesReplaced), "bytes/op")
				})
			}
		})
	}
}

func scatteredProse(runs int) (old, next *Node, bytesReplaced int) {
	old, next = &Node{Type: "doc"}, &Node{Type: "doc"}
	words := strings.Repeat(" words", ((1<<20)/(2*runs)-32)/len(" words"))
	for i := range runs {
		kept, written := fmt.Sprintf("Kept paragraph %d%s.", i, words), fmt.Sprintf("New paragraph %d%s.", i, words)
		old.Children = append(old.Children, heading(2, fmt.Sprintf("Old heading %d%s", i, words)), paragraph(kept))
		next.Children = append(next.Children, paragraph(written), paragraph(kept))
		bytesReplaced += len(written + "\n\n")
	}
	EnsureBlockIDs(old)
	EnsureBlockIDs(next)
	return old, next, bytesReplaced
}

func scatteredSeed(tree *Node) (*crdt.Doc, *crdt.YXmlFragment, error) {
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	return doc, fragment, updateDocument(doc, fragment, tree)
}

func alternatingBlocks(blocks int) *Node {
	doc := &Node{Type: "doc"}
	for range blocks / 2 {
		doc.Children = append(doc.Children, heading(1, ""), paragraph("a"))
	}
	EnsureBlockIDs(doc)
	return doc
}

func alternatingDocument(t testing.TB, blocks int) (*crdt.Doc, *crdt.YXmlFragment, error) {
	t.Helper()
	return scatteredSeed(alternatingBlocks(blocks))
}

func scatteredReplacement(t testing.TB, tree *Node) ValidDocument {
	t.Helper()
	want, err := ValidateDocument(tree, "scattered replacement")
	if err != nil {
		t.Fatal(err)
	}
	return want
}

func replaceScattered(doc *crdt.Doc, fragment *crdt.YXmlFragment, want ValidDocument) error {
	return doc.TransactE(func(txn *crdt.Transaction) error { return UpdateDocument(txn, fragment, want, want.Node()) })
}

func TestReplacingEveryOtherBlockKeepsTheKeptBlocksItems(t *testing.T) {
	t.Parallel()
	const runs = 8
	doc, fragment, err := alternatingDocument(t, 2*runs)
	if err != nil {
		t.Fatal(err)
	}
	itemAt := func(index int) crdt.ID {
		t.Helper()
		item := crdt.CreateRelativePositionFromIndex(fragment, index, 0).Item
		if item == nil {
			t.Fatalf("block %d has no Yjs item", index)
		}
		return *item
	}
	var before [2 * runs]crdt.ID
	for index := range before {
		before[index] = itemAt(index)
	}

	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	const editedIndex = 7
	peerBlock := peer.GetXmlFragment("prosemirror").Children()[editedIndex].(*crdt.YXmlElement)
	peerText := peerBlock.Children()[0].(*crdt.YXmlText)
	clock := peer.StateVector()
	peer.Transact(func(txn *crdt.Transaction) { peerText.Insert(txn, 1, " from the peer", nil) })
	peerUpdate := crdt.EncodeStateAsUpdateV1(peer, clock)

	want := scatteredReplacement(t, paragraphsOf(slices.Repeat([]string{"a"}, 2*runs)...))
	if err := replaceScattered(doc, fragment, want); err != nil {
		t.Fatal(err)
	}
	for index, old := range before {
		if same := itemAt(index) == old; same != (index%2 == 1) {
			t.Errorf("block %d kept its Yjs item %v: %t, want %t", index, old, same, index%2 == 1)
		}
	}
	if err := crdt.ApplyUpdateV1(doc, peerUpdate, nil); err != nil {
		t.Fatal(err)
	}
	got, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	merged := slices.Repeat([]string{"a"}, 2*runs)
	merged[editedIndex] = "a from the peer"
	if !got.Equal(paragraphsOf(merged...)) {
		blocks, err := got.JSON()
		t.Errorf("merged document = %s (%v), want just the peer's edit at kept block %d in the replacement", blocks, err, editedIndex)
	}
}
