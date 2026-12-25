package pmdoc

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// BenchmarkUpdateReplacingEveryOtherBlock times UpdateDocument, the whole-document writer, over
// the scattered replacements (benchmarkScatteredReplace).
func BenchmarkUpdateReplacingEveryOtherBlock(b *testing.B) {
	benchmarkScatteredReplace(b, func(int) scatteredWrite { return replaceScattered })
}

// scatteredWrite writes want over the document fragment holds.
type scatteredWrite func(doc *crdt.Doc, fragment *crdt.YXmlFragment, want ValidDocument) error

// benchmarkScatteredReplace times the write writer gives for a replacement of every other block
// in runs runs, on the alternating document and on the 1 MiB one (scatteredDocuments), and
// reports the time per replaced run. The seed, its kept ids, the replacement and the write are
// built outside the timer, and the garbage of building them is collected there too, so that no
// collection of it runs inside a timed write.
func benchmarkScatteredReplace(b *testing.B, writer func(runs int) scatteredWrite) {
	for _, shape := range scatteredShapes {
		b.Run(shape, func(b *testing.B) {
			for _, runs := range []int{64, 128, 256, 512} {
				b.Run(fmt.Sprintf("runs=%d", runs), func(b *testing.B) {
					old, next, bytesReplaced := scatteredDocuments(shape, runs)
					want := scatteredReplacement(b, next)
					write := writer(runs)
					for b.Loop() {
						b.StopTimer()
						doc, fragment, err := scatteredSeed(old)
						if err != nil {
							b.Fatal(err)
						}
						scatteredKeptIDs(b, fragment, want)
						runtime.GC()
						b.StartTimer()
						if err := write(doc, fragment, want); err != nil {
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

var scatteredShapes = []string{"alternating", "1MiB"}

func scatteredDocuments(shape string, runs int) (old, next string, bytesReplaced int) {
	if shape == "alternating" {
		return strings.Repeat("#\n\na\n\n", runs), strings.Repeat("a\n\n", 2*runs), runs * len("a\n\n")
	}
	return scatteredProse(runs)
}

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

func replaceScattered(doc *crdt.Doc, fragment *crdt.YXmlFragment, want ValidDocument) error {
	return doc.TransactE(func(txn *crdt.Transaction) error { return UpdateDocument(txn, fragment, want, want.Node()) })
}

// keptItemWriter is one writer TestReplacingEveryOtherBlockKeepsTheKeptBlocksItems holds, a
// subtest of its own: the write writer gives for a replacement of runs runs, t failing where the
// write cannot be set up.
type keptItemWriter struct {
	name   string
	writer func(t testing.TB, runs int) scatteredWrite
}

// keptItemWriters holds UpdateDocument alone here because the edit-cost Job runs this file at the
// child base, which has no other writer; scattered_replace_blocks_bench_test.go, which the Job
// runs only at the head, appends the head's block writers.
var keptItemWriters = []keptItemWriter{
	{name: "UpdateDocument", writer: func(testing.TB, int) scatteredWrite { return replaceScattered }},
}

// TestReplacingEveryOtherBlockKeepsTheKeptBlocksItems holds each writer of keptItemWriters to
// replacingEveryOtherBlockKeepsItems, one subtest each.
func TestReplacingEveryOtherBlockKeepsTheKeptBlocksItems(t *testing.T) {
	t.Parallel()
	for _, kept := range keptItemWriters {
		t.Run(kept.name, func(t *testing.T) {
			t.Parallel()
			replacingEveryOtherBlockKeepsItems(t, func(runs int) scatteredWrite { return kept.writer(t, runs) })
		})
	}
}

// replacingEveryOtherBlockKeepsItems checks the write writer gives for a replacement of every
// other block of an alternating document: each kept block keeps its Yjs item and each replaced
// block gets a new one, and a peer's edit of a kept block, made before the write, merges into the
// written document.
func replacingEveryOtherBlockKeepsItems(t *testing.T, writer func(runs int) scatteredWrite) {
	t.Helper()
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
	if err := writer(runs)(doc, fragment, want); err != nil {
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
