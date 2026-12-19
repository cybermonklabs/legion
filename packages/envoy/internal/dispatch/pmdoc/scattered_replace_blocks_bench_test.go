package pmdoc

import (
	"errors"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// BenchmarkUpdateDocumentBlocksReplacingEveryOtherBlock times UpdateDocumentBlocks, the writer of
// an agent edit, over the scattered replacements of BenchmarkUpdateReplacingEveryOtherBlock, with
// the runs that describe each replacement (scatteredRuns).
func BenchmarkUpdateDocumentBlocksReplacingEveryOtherBlock(b *testing.B) {
	benchmarkScatteredReplace(b, replaceScatteredBlocks)
}

// BenchmarkUpdateDocumentBlocksWalkingPerChangedBlock is the negative control of the two
// scattered-replace benchmarks: UpdateDocumentBlocks after one walk of the fragment's children for
// each block it changes, which costs the whole document for each run. Where the benchmarks can see
// such a walk, its time per run at 512 runs reads more than 1.5 times its time at 64.
func BenchmarkUpdateDocumentBlocksWalkingPerChangedBlock(b *testing.B) {
	benchmarkScatteredReplace(b, replaceScatteredBlocksWalkingPerBlock)
}

// scatteredRuns is the change of a scattered replacement of runs runs: each heading changed into a
// paragraph, and each paragraph after it kept.
func scatteredRuns(runs int) []BlockRun {
	changes := make([]BlockRun, 0, 2*runs)
	for range runs {
		changes = append(changes, BlockRun{Edit: BlockChanged, Blocks: 1}, BlockRun{Edit: BlockKept, Blocks: 1})
	}
	return changes
}

// replaceScatteredBlocks writes a scattered replacement of runs runs with UpdateDocumentBlocks.
func replaceScatteredBlocks(runs int) scatteredWrite {
	changes := scatteredRuns(runs)
	return func(doc *crdt.Doc, fragment *crdt.YXmlFragment, want ValidDocument) error {
		return doc.TransactE(func(txn *crdt.Transaction) error { return UpdateDocumentBlocks(txn, fragment, want, changes) })
	}
}

// replaceScatteredBlocksWalkingPerBlock is replaceScatteredBlocks after one walk of the fragment's
// children for each block the change writes, in the same transaction. A walk that counts no child
// is an error, so the walks are not dropped.
func replaceScatteredBlocksWalkingPerBlock(runs int) scatteredWrite {
	changes := scatteredRuns(runs)
	return func(doc *crdt.Doc, fragment *crdt.YXmlFragment, want ValidDocument) error {
		return doc.TransactE(func(txn *crdt.Transaction) error {
			for _, change := range changes {
				if change.Edit != BlockChanged {
					continue
				}
				for range change.Blocks {
					if len(fragment.Children()) == 0 {
						return errors.New("the walk before a changed block counts no child")
					}
				}
			}
			return UpdateDocumentBlocks(txn, fragment, want, changes)
		})
	}
}

// scatteredWriters are the writers the scattered-replace benchmarks time.
var scatteredWriters = map[string]func(runs int) scatteredWrite{
	"UpdateDocument":                    func(int) scatteredWrite { return replaceScattered },
	"UpdateDocumentBlocks":              replaceScatteredBlocks,
	"UpdateDocumentBlocks after a walk": replaceScatteredBlocksWalkingPerBlock,
}

// TestEachScatteredWriterWritesTheReplacement: on each document the scattered-replace benchmarks
// time, each writer leaves the replacement, so each benchmark times the whole write.
func TestEachScatteredWriterWritesTheReplacement(t *testing.T) {
	t.Parallel()
	const runs = 64
	for _, shape := range scatteredShapes {
		old, next, _ := scatteredDocuments(shape, runs)
		want := scatteredReplacement(t, next)
		for name, writer := range scatteredWriters {
			doc, fragment, err := scatteredSeed(old)
			if err != nil {
				t.Fatal(err)
			}
			scatteredKeptIDs(t, fragment, want)
			if err := writer(runs)(doc, fragment, want); err != nil {
				t.Fatalf("%s, %s: %v", shape, name, err)
			}
			got, err := Read(fragment)
			if err != nil {
				t.Fatalf("%s, %s: reading the written document: %v", shape, name, err)
			}
			if !got.Equal(want.Node()) {
				t.Errorf("%s, %s: the write leaves another document than the replacement", shape, name)
			}
		}
	}
}

// TestUpdateDocumentBlocksReplacingEveryOtherBlockKeepsTheKeptBlocksItems asks of
// UpdateDocumentBlocks, and of the benchmarks' control writer, what
// TestReplacingEveryOtherBlockKeepsTheKeptBlocksItems asks of UpdateDocument. The kept blocks of
// the replacement carry the ids of the blocks they keep, as UpdateDocumentBlocks' caller
// guarantees.
func TestUpdateDocumentBlocksReplacingEveryOtherBlockKeepsTheKeptBlocksItems(t *testing.T) {
	t.Parallel()
	for name, writer := range scatteredWriters {
		if name == "UpdateDocument" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			replacingEveryOtherBlockKeepsItems(t, func(runs int) scatteredWrite {
				write := writer(runs)
				return func(doc *crdt.Doc, fragment *crdt.YXmlFragment, want ValidDocument) error {
					scatteredKeptIDs(t, fragment, want)
					return write(doc, fragment, want)
				}
			})
		})
	}
}
