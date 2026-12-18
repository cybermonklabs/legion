package pmdoc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func BenchmarkUpdateReplacingEveryOtherBlock(b *testing.B) {
	for _, shape := range []string{"alternating", "1MiB"} {
		b.Run(shape, func(b *testing.B) {
			for _, runs := range []int{64, 128, 256, 512} {
				b.Run(fmt.Sprintf("runs=%d", runs), func(b *testing.B) {
					var old, next string
					bytesReplaced := runs * len("a\n\n")
					if shape == "alternating" {
						old, next = strings.Repeat("#\n\na\n\n", runs), strings.Repeat("a\n\n", 2*runs)
					} else {
						old, next, bytesReplaced = scatteredProse(runs)
					}
					want := scatteredReplacement(b, next)
					for b.Loop() {
						b.StopTimer()
						doc, fragment, err := scatteredSeed(old)
						if err != nil {
							b.Fatal(err)
						}
						scatteredKeptIDs(b, fragment, want)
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

// scatteredProse holds the size near a MiB by changing each block's length, not by adding
// blocks. Count the input markdown bytes of the replaced blocks, including their separators.
func scatteredProse(runs int) (old, next string, bytesReplaced int) {
	var before, after strings.Builder
	words := strings.Repeat(" words", ((1<<20)/(2*runs)-32)/len(" words"))
	for i := range runs {
		kept := fmt.Sprintf("Kept paragraph %d%s.\n\n", i, words)
		fmt.Fprintf(&before, "## Old heading %d%s\n\n", i, words)
		before.WriteString(kept)
		written, _ := fmt.Fprintf(&after, "New paragraph %d%s.\n\n", i, words)
		bytesReplaced += written
		after.WriteString(kept)
	}
	return before.String(), after.String(), bytesReplaced
}

func scatteredSeed(markdown string) (*crdt.Doc, *crdt.YXmlFragment, error) {
	tree, err := ParseRendering(markdown)
	if err != nil {
		return nil, nil, err
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	return doc, fragment, updateDocument(doc, fragment, tree)
}

// alternatingDocument is a document of blocks top-level blocks, headings and paragraphs in turn.
func alternatingDocument(blocks int) (*crdt.Doc, *crdt.YXmlFragment, error) {
	return scatteredSeed(strings.Repeat("#\n\na\n\n", blocks/2))
}

// The independently parsed target has fresh ids, but an upload leaves the kept paragraphs'
// identities unchanged. Use each iteration's own seed so those rewrites are not measured.
func scatteredKeptIDs(t testing.TB, fragment *crdt.YXmlFragment, want ValidDocument) {
	t.Helper()
	children := fragment.Children()
	if len(children) != len(want.Node().Children) {
		t.Fatalf("seed has %d blocks, replacement has %d", len(children), len(want.Node().Children))
	}
	for index := 1; index < len(children); index += 2 {
		paragraph, ok := children[index].(*crdt.YXmlElement)
		if !ok || paragraph.NodeName != "paragraph" || want.Node().Children[index].Type != "paragraph" {
			t.Fatalf("kept block %d is not a paragraph in both trees", index)
		}
		id, ok := paragraph.GetAttribute(BlockIDAttr)
		if !ok || id == "" {
			t.Fatalf("kept paragraph %d has no block id", index)
		}
		want.Node().Children[index].SetID(id)
	}
}

func scatteredReplacement(t testing.TB, markdown string) ValidDocument {
	t.Helper()
	tree, err := ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	want, err := ValidateDocument(tree, "scattered replacement")
	if err != nil {
		t.Fatal(err)
	}
	return want
}

// replaceScattered writes want over the document fragment holds, judged against want itself: it
// holds no typed block, so the judgement reads nothing.
func replaceScattered(doc *crdt.Doc, fragment *crdt.YXmlFragment, want ValidDocument) error {
	return doc.TransactE(func(txn *crdt.Transaction) error { return UpdateDocument(txn, fragment, want, want.Node()) })
}

func TestReplacingEveryOtherBlockKeepsTheKeptBlocksItems(t *testing.T) {
	t.Parallel()
	const runs = 8
	doc, fragment, err := alternatingDocument(2 * runs)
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

	want := scatteredReplacement(t, strings.Repeat("a\n\n", 2*runs))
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
	merged := strings.Repeat("a\n\n", editedIndex) + "a from the peer\n\n" + strings.Repeat("a\n\n", 2*runs-editedIndex-1)
	if !got.Equal(scatteredReplacement(t, merged).Node()) {
		markdown, err := Render(got)
		t.Errorf("merged document = %q (%v), want just the peer's edit at kept block %d in the replacement", markdown, err, editedIndex)
	}
}
